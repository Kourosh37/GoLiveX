& {
    $ErrorActionPreference = 'Stop'
    $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($cpu) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "Unsupported architecture: $cpu" }
    }
    $base = 'https://github.com/Kourosh37/GoLiveX/releases/latest/download'
    if ($env:GLX_SOURCE -eq 'forgejo') {
        $release = Invoke-RestMethod -Uri 'https://git.dev37.ir/api/v1/repos/kourosh/GoLiveX/releases/latest'
        $tag = $release.tag_name
        if ($tag -cnotmatch '^v[0-9]+\.[0-9]+\.[0-9]+$') { throw 'No stable Forgejo release found' }
        $base = "https://git.dev37.ir/kourosh/GoLiveX/releases/download/$tag"
    }
    $name = "glx-windows-$arch.exe"
    $bin = Join-Path $env:LOCALAPPDATA 'GoLiveX\bin'
    New-Item -ItemType Directory -Force -Path $bin | Out-Null
    $temp = Join-Path $bin ("glx-" + [guid]::NewGuid() + ".exe")
    try {
        Write-Host "GoLiveX | Installing for windows/$arch"
        Write-Host 'Fetching release checksums...'
        $manifest = (Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS").Content
        if ($manifest -is [byte[]]) { $manifest = [Text.Encoding]::UTF8.GetString($manifest) }
        Write-Host "Downloading $name..."
        $request = [Net.WebRequest]::Create("$base/$name")
        $response = $request.GetResponse()
        try {
            $total = $response.ContentLength
            $stream = $response.GetResponseStream()
            $output = [IO.File]::Create($temp)
            try {
                $buffer = New-Object byte[] 65536
                $received = 0
                $timer = [Diagnostics.Stopwatch]::StartNew()
                while (($count = $stream.Read($buffer, 0, $buffer.Length)) -gt 0) {
                    $output.Write($buffer, 0, $count)
                    $received += $count
                    if ($timer.ElapsedMilliseconds -ge 100 -or $received -eq $total) {
                        $status = '{0:N2} MiB' -f ($received / 1MB)
                        $percent = -1
                        if ($total -gt 0) {
                            $percent = [Math]::Floor(100 * $received / $total)
                            $status += ' / {0:N2} MiB ({1}%)' -f ($total / 1MB), $percent
                        }
                        Write-Progress -Activity 'GoLiveX | Download' -Status $status -PercentComplete $percent
                        $timer.Restart()
                    }
                }
            } finally { $output.Dispose() }
        } finally {
            $response.Dispose()
            Write-Progress -Activity 'GoLiveX | Download' -Completed
        }
        Write-Host ('Downloaded {0:N2} MiB' -f ($received / 1MB))
        $digest = (Get-FileHash -Algorithm SHA256 $temp).Hash
        if (($manifest -split '\r?\n') -notcontains "$digest  $name") { throw 'SHA-256 verification failed' }
        Write-Host '[OK] SHA-256 verified'
        $release = & $temp version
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
        Write-Host "[OK] Installed $release | PATH ready"
    } finally {
        Remove-Item -LiteralPath $temp -Force -ErrorAction SilentlyContinue
    }
}
