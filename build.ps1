# Builds static binaries into dist/.
$env:CGO_ENABLED = '0'
try {
    foreach ($t in 'linux/amd64', 'linux/arm64', 'windows/amd64') {
        $env:GOOS, $env:GOARCH = $t -split '/'
        $ext = if ($env:GOOS -eq 'windows') { '.exe' }
        go build -C $PSScriptRoot -trimpath -ldflags '-s -w' -o "dist/cd2-$env:GOOS-$env:GOARCH$ext" .
        if ($LASTEXITCODE) { throw "build failed for $t" }
    }
}
finally {
    Remove-Item Env:CGO_ENABLED, Env:GOOS, Env:GOARCH
}
