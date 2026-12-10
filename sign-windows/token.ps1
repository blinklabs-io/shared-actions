# Get-KmsToken returns a Google Cloud OAuth token for jsign's Cloud KMS
# keystore. A service account key written by google-github-actions/auth is
# exchanged at the OAuth endpoint here, as gcloud itself would do, because
# gcloud is no longer published for Windows on Arm (593.0.0 onwards). Any other
# credential still goes through gcloud.
function Get-KmsToken {
    param([string]$CredentialsFile = $env:GOOGLE_APPLICATION_CREDENTIALS)
    if ($CredentialsFile -and (Test-Path -LiteralPath $CredentialsFile -PathType Leaf)) {
        $key = Get-Content -Raw -LiteralPath $CredentialsFile | ConvertFrom-Json
        if ($key.type -eq 'service_account') { return Get-ServiceAccountToken -Key $key }
    }
    $token = & gcloud auth print-access-token
    if ($LASTEXITCODE -ne 0 -or -not $token) { throw 'Could not obtain a Google Cloud token.' }
    $token
}

function ConvertTo-Base64Url([byte[]]$Bytes) {
    [Convert]::ToBase64String($Bytes).TrimEnd('=').Replace('+', '-').Replace('/', '_')
}

function Get-ServiceAccountToken {
    param([Parameter(Mandatory)]$Key)
    # The signed assertion grants a token to whoever receives it, so it only
    # goes to Google's endpoint, whatever the key file names.
    $endpoint = 'https://oauth2.googleapis.com/token'
    if ($Key.token_uri -and $Key.token_uri -ne $endpoint) {
        throw "Unexpected token endpoint in the service account key: $($Key.token_uri)"
    }
    if (-not $Key.client_email -or -not $Key.private_key) { throw 'Incomplete service account key.' }
    $header = [ordered]@{ alg = 'RS256'; typ = 'JWT' }
    if ($Key.private_key_id) { $header.kid = $Key.private_key_id }
    $now = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
    $claims = [ordered]@{
        iss = $Key.client_email
        scope = 'https://www.googleapis.com/auth/cloud-platform'
        aud = $endpoint
        iat = $now
        exp = $now + 3600
    }
    $unsigned = (ConvertTo-Base64Url ([Text.Encoding]::UTF8.GetBytes(($header | ConvertTo-Json -Compress)))) + '.' +
        (ConvertTo-Base64Url ([Text.Encoding]::UTF8.GetBytes(($claims | ConvertTo-Json -Compress))))
    $rsa = [Security.Cryptography.RSA]::Create()
    try {
        $rsa.ImportFromPem($Key.private_key)
        $signature = $rsa.SignData([Text.Encoding]::ASCII.GetBytes($unsigned),
            [Security.Cryptography.HashAlgorithmName]::SHA256, [Security.Cryptography.RSASignaturePadding]::Pkcs1)
    } finally {
        $rsa.Dispose()
    }
    $response = Invoke-RestMethod -Method Post -Uri $endpoint -Body @{
        grant_type = 'urn:ietf:params:oauth:grant-type:jwt-bearer'
        assertion = $unsigned + '.' + (ConvertTo-Base64Url $signature)
    }
    if (-not $response.access_token) { throw 'The OAuth endpoint returned no token.' }
    $response.access_token
}
