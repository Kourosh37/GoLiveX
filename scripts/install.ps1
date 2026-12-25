& {
    $ErrorActionPreference = 'Stop'
    $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($cpu) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "Unsupported architecture: $cpu" }
    }
    $base = 'https://github.com/Kourosh37/GoLiveX/releases/latest/download'
    $name = "glx-windows-$arch.exe"
    $bin = Join-Path $env:LOCALAPPDATA 'GoLiveX\bin'
    New-Item -ItemType Directory -Force -Path $bin | Out-Null
    $temp = Join-Path $bin ("glx-" + [guid]::NewGuid() + ".exe")
    try {
        $manifest = (Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS").Content
        if ($manifest -is [byte[]]) { $manifest = [Text.Encoding]::UTF8.GetString($manifest) }
        Invoke-WebRequest -UseBasicParsing "$base/$name" -OutFile $temp
        $digest = (Get-FileHash -Algorithm SHA256 $temp).Hash
        if (($manifest -split '\r?\n') -notcontains "$digest  $name") { throw 'SHA-256 verification failed' }
        & $temp version
        if ($LASTEXITCODE -ne 0) { throw 'Cannot run glx' }
        $target = Join-Path $bin 'glx.exe'
        if (Test-Path $target) {
            [IO.File]::Replace($temp, $target, "$temp.bak")
            Remove-Item -LiteralPath "$temp.bak"
        }
        else { [IO.File]::Move($temp, $target) }
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        if (($userPath -split ';') -notcontains $bin) {
            [Environment]::SetEnvironmentVariable('Path', "$bin;$userPath", 'User')
        }
        if (($env:Path -split ';') -notcontains $bin) { $env:Path = "$bin;$env:Path" }
    } finally {
        Remove-Item -LiteralPath $temp -Force -ErrorAction SilentlyContinue
    }
}
