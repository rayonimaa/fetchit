@echo off
setlocal enabledelayedexpansion

if not exist "dist" mkdir dist

echo Building dist\fetchit-windows-amd64.exe...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -ldflags "-s -w" -o dist\fetchit-windows-amd64.exe .
if errorlevel 1 exit /b 1

echo Building dist\fetchit-windows-arm64.exe...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=arm64
go build -ldflags "-s -w" -o dist\fetchit-windows-arm64.exe .
if errorlevel 1 exit /b 1

echo Building dist\fetchit-linux-amd64...
set CGO_ENABLED=0
set GOOS=linux
set GOARCH=amd64
go build -ldflags "-s -w" -o dist\fetchit-linux-amd64 .
if errorlevel 1 exit /b 1

echo Building dist\fetchit-linux-arm64...
set CGO_ENABLED=0
set GOOS=linux
set GOARCH=arm64
go build -ldflags "-s -w" -o dist\fetchit-linux-arm64 .
if errorlevel 1 exit /b 1

echo Building dist\fetchit-darwin-amd64...
set CGO_ENABLED=0
set GOOS=darwin
set GOARCH=amd64
go build -ldflags "-s -w" -o dist\fetchit-darwin-amd64 .
if errorlevel 1 exit /b 1

echo Building dist\fetchit-darwin-arm64...
set CGO_ENABLED=0
set GOOS=darwin
set GOARCH=arm64
go build -ldflags "-s -w" -o dist\fetchit-darwin-arm64 .
if errorlevel 1 exit /b 1

set GOOS=
set GOARCH=
set CGO_ENABLED=
if "%PKG_VERSION%"=="" set PKG_VERSION=1.3.0
if not exist "dist\installers" mkdir dist\installers

where nfpm >nul 2>&1
if not errorlevel 1 (
    set "NFPM_CMD=nfpm"
) else (
    set "NFPM_CMD=go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0"
)

for %%a in (amd64 arm64) do (
    echo Packaging Linux %%a ^(.deb, .rpm^)...
    %NFPM_CMD% package -f installers\nfpm-%%a.yaml -p deb -t dist\installers\fetchit-linux-%%a.deb
    if errorlevel 1 exit /b 1
    %NFPM_CMD% package -f installers\nfpm-%%a.yaml -p rpm -t dist\installers\fetchit-linux-%%a.rpm
    if errorlevel 1 exit /b 1
)

set "ISCC_EXE="
where iscc >nul 2>&1 && set "ISCC_EXE=iscc"
if not defined ISCC_EXE if exist "C:\Program Files (x86)\Inno Setup 6\ISCC.exe" set "ISCC_EXE=C:\Program Files (x86)\Inno Setup 6\ISCC.exe"
if defined ISCC_EXE (
    "%ISCC_EXE%" /DArch=amd64 /DVersion=%PKG_VERSION% installers\windows\fetchit.iss
    if errorlevel 1 exit /b 1
    "%ISCC_EXE%" /DArch=arm64 /DVersion=%PKG_VERSION% installers\windows\fetchit.iss
    if errorlevel 1 exit /b 1
) else (
    echo [skip] Inno Setup ^(ISCC.exe^) not found — Windows installers unbuilt
)
echo [skip] macOS .pkg requires macOS ^(pkgbuild/productbuild^) — unbuilt

echo Installing locally to user CLI...
for /f "usebackq tokens=*" %%i in (`go env GOPATH`) do (
    if not exist "%%i\bin" mkdir "%%i\bin"
    copy /y dist\fetchit-windows-amd64.exe "%%i\bin\fetchit.exe" >nul
)
if exist "%USERPROFILE%\go\bin" (
    copy /y dist\fetchit-windows-amd64.exe "%USERPROFILE%\go\bin\fetchit.exe" >nul
)
if exist "%USERPROFILE%\.local\bin" (
    copy /y dist\fetchit-windows-amd64.exe "%USERPROFILE%\.local\bin\fetchit.exe" >nul
)

echo Done! All binaries built in dist\ and installed locally to CLI.
