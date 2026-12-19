# es9s Windows installer
# Usage: irm https://raw.githubusercontent.com/GBerghoff/es9s/main/install.ps1 | iex
# Optional env vars: $env:ES9S_VERSION = "v0.1.0"; $env:ES9S_INSTALL_DIR = "$HOME\.local\bin"
& {
    $ErrorActionPreference = "Stop"
    $ProgressPreference = "SilentlyContinue"
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $Repo = "GBerghoff/es9s"
    $Binary = "es9s.exe"
    $Version = if ($env:ES9S_VERSION) { $env:ES9S_VERSION.Trim() } elseif ($env:VERSION) { $env:VERSION.Trim() } else { "" }
    $InstallDir = if ($env:ES9S_INSTALL_DIR) { $env:ES9S_INSTALL_DIR.Trim() } else { Join-Path $env:LOCALAPPDATA "es9s\bin" }
    if ($InstallDir -eq "~") {
        $InstallDir = $HOME
    } elseif ($InstallDir.StartsWith("~\") -or $InstallDir.StartsWith("~/")) {
        $InstallDir = Join-Path $HOME $InstallDir.Substring(2)
    }
    $InstallDir = [System.IO.Path]::GetFullPath($InstallDir)

    $archEnv = [Environment]::GetEnvironmentVariable("PROCESSOR_ARCHITECTURE", [EnvironmentVariableTarget]::Machine)
    if (-not $archEnv) {
        $archEnv = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    }
    switch ($archEnv.ToUpperInvariant()) {
        "AMD64" { $Arch = "amd64" }
        "ARM64" { $Arch = "arm64" }
        default { throw "Unsupported Windows architecture: $archEnv" }
    }

    if (-not $Version -or $Version -eq "latest") {
        # Resolve latest tag via HTTP 302 redirect on github.com to avoid 60/hr api.github.com rate limits.
        $req = [System.Net.HttpWebRequest]::Create("https://github.com/$Repo/releases/latest")
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "es9s-installer"
        try {
            $resp = $req.GetResponse()
        } catch [System.Net.WebException] {
            $resp = $_.Exception.Response
        }
        if ($resp -and $resp.Headers["Location"]) {
            $loc = $resp.Headers["Location"]
            $resp.Close()
            if ($loc -match "/releases/tag/([^/?#]+)") {
                $Version = $Matches[1]
            }
        } elseif ($resp) {
            $resp.Close()
        }
        if (-not $Version -or $Version -eq "latest") {
            $tok = if ($env:GITHUB_TOKEN) { $env:GITHUB_TOKEN } elseif ($env:GH_TOKEN) { $env:GH_TOKEN } else { "" }
            if ($tok) {
                $headers = @{
                    "User-Agent"    = "es9s-installer"
                    "Authorization" = "Bearer $tok"
                }
                try {
                    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers $headers
                    $Version = $release.tag_name
                } catch {
                }
            }
        }
    }
    if (-not $Version -or $Version -eq "latest") {
        throw "Failed to resolve latest es9s release tag (set `$env:ES9S_VERSION to install a specific tag)."
    }

    $VerNoV = $Version.TrimStart('v')
    $Version = "v$VerNoV"
    $ArchiveName = "es9s_${VerNoV}_windows_${Arch}.zip"
    $BaseUrl = "https://github.com/$Repo/releases/download/$Version"

    $TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("es9s-install-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Force -Path $TempDir | Out-Null

    try {
        $ArchivePath = Join-Path $TempDir $ArchiveName
        $ChecksumsPath = Join-Path $TempDir "checksums.txt"

        Write-Host "Downloading es9s $Version (windows/$Arch)..."
        Invoke-WebRequest -Uri "$BaseUrl/$ArchiveName" -OutFile $ArchivePath -UseBasicParsing
        Invoke-WebRequest -Uri "$BaseUrl/checksums.txt" -OutFile $ChecksumsPath -UseBasicParsing

        $Expected = $null
        foreach ($line in Get-Content -LiteralPath $ChecksumsPath) {
            if ($line -match ("^\s*([0-9a-fA-F]{64})\s+\*?" + [regex]::Escape($ArchiveName) + "\s*$")) {
                $Expected = $Matches[1].ToLowerInvariant()
                break
            }
        }
        if (-not $Expected) {
            throw "Checksum entry for $ArchiveName not found in checksums.txt."
        }

        $Actual = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($Actual -ne $Expected) {
            throw "Checksum mismatch for $ArchiveName (expected $Expected, got $Actual)."
        }

        Expand-Archive -LiteralPath $ArchivePath -DestinationPath $TempDir -Force
        New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
        $SrcPath = Join-Path $TempDir $Binary
        $DestPath = Join-Path $InstallDir $Binary
        $OldPath = "$DestPath.old"
        if (Test-Path -LiteralPath $OldPath) {
            Remove-Item -Force -LiteralPath $OldPath -ErrorAction SilentlyContinue
            if (Test-Path -LiteralPath $OldPath) {
                $OldPath = "$DestPath.old.$PID"
            }
        }
        $MovedExisting = $false
        if (Test-Path -LiteralPath $DestPath) {
            Move-Item -Force -LiteralPath $DestPath -Destination $OldPath
            $MovedExisting = $true
        }
        try {
            Copy-Item -LiteralPath $SrcPath -Destination $DestPath -Force
        } catch {
            if ($MovedExisting -and -not (Test-Path -LiteralPath $DestPath) -and (Test-Path -LiteralPath $OldPath)) {
                Move-Item -Force -LiteralPath $OldPath -Destination $DestPath -ErrorAction SilentlyContinue
            }
            throw
        }
        if ($MovedExisting) {
            Remove-Item -Force -LiteralPath $OldPath -ErrorAction SilentlyContinue
        }
        Unblock-File -LiteralPath $DestPath -ErrorAction SilentlyContinue

        $normInstall = $InstallDir.TrimEnd('\')
        $regKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey("Environment", $true)
        try {
            $rawUserPath = ""
            if ($regKey) {
                $val = $regKey.GetValue("Path", "", [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
                if ($null -ne $val) { $rawUserPath = [string]$val }
            }
            $segments = @($rawUserPath -split ';' | Where-Object { $_.Trim() -ne "" })
            $alreadyPresent = $false
            foreach ($seg in $segments) {
                $expanded = [Environment]::ExpandEnvironmentVariables($seg).TrimEnd('\')
                if ([string]::Equals($expanded, $normInstall, [System.StringComparison]::OrdinalIgnoreCase)) {
                    $alreadyPresent = $true
                    break
                }
            }
            if (-not $alreadyPresent -and $regKey) {
                $newSegments = @($segments) + @($InstallDir)
                $newPath = ($newSegments -join ';')
                $regKey.SetValue("Path", $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
                try {
                    if (-not ("Es9sNative.EnvBroadcast" -as [type])) {
                        Add-Type -Namespace Es9sNative -Name EnvBroadcast -MemberDefinition '[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)] public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);'
                    }
                    $resPtr = [UIntPtr]::Zero
                    [void][Es9sNative.EnvBroadcast]::SendMessageTimeout([IntPtr]0xffff, 0x001A, [UIntPtr]::Zero, "Environment", 0x0002, 5000, [ref]$resPtr)
                } catch {
                }
                Write-Host "Added $InstallDir to user PATH (open a new terminal to pick it up)."
            }
        } finally {
            if ($regKey) { $regKey.Dispose() }
        }

        $procSegments = @($env:Path -split ';' | Where-Object { $_.Trim() -ne "" })
        $inProc = $false
        foreach ($seg in $procSegments) {
            if ([string]::Equals($seg.TrimEnd('\'), $normInstall, [System.StringComparison]::OrdinalIgnoreCase)) {
                $inProc = $true
                break
            }
        }
        if (-not $inProc) {
            $env:Path = if ($env:Path) { "$env:Path;$InstallDir" } else { $InstallDir }
        }
        if ($env:GITHUB_PATH) {
            [System.IO.File]::AppendAllLines($env:GITHUB_PATH, [string[]]@($InstallDir), (New-Object System.Text.UTF8Encoding($false)))
        }

        Write-Host "Installed es9s $Version to $DestPath"
        Write-Host "Run 'es9s --help' to get started."
    } finally {
        Remove-Item -Recurse -Force -LiteralPath $TempDir -ErrorAction SilentlyContinue
    }
}
