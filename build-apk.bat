@echo off
setlocal enabledelayedexpansion

cd /d "%~dp0"
if "%PKG_VERSION%"=="" set "PKG_VERSION=1.3.0"
if "%VERSION_CODE%"=="" set "VERSION_CODE=1"

rem Session-only Android SDK resolution
set "RESOLVED_SDK="
if defined ANDROID_HOME if exist "%ANDROID_HOME%\platforms" set "RESOLVED_SDK=%ANDROID_HOME%"
if not defined RESOLVED_SDK if defined ANDROID_SDK_ROOT if exist "%ANDROID_SDK_ROOT%\platforms" set "RESOLVED_SDK=%ANDROID_SDK_ROOT%"
if not defined RESOLVED_SDK if exist "android\local.properties" (
    for /f "usebackq tokens=1,* delims==" %%A in ("android\local.properties") do (
        if "%%A"=="sdk.dir" (
            set "RAW_SDK=%%B"
            set "RAW_SDK=!RAW_SDK:\\=\!"
            set "RAW_SDK=!RAW_SDK:\:=:!"
            if exist "!RAW_SDK!\platforms" set "RESOLVED_SDK=!RAW_SDK!"
        )
    )
)
if not defined RESOLVED_SDK if exist "D:\server\dependencies\android\platforms" set "RESOLVED_SDK=D:\server\dependencies\android"
if not defined RESOLVED_SDK if exist "%LOCALAPPDATA%\Android\Sdk\platforms" set "RESOLVED_SDK=%LOCALAPPDATA%\Android\Sdk"

if not defined RESOLVED_SDK (
    echo Error: Android SDK not found. Configure ANDROID_HOME or android\local.properties.
    exit /b 1
)
set "ANDROID_HOME=%RESOLVED_SDK%"
set "ANDROID_SDK_ROOT=%RESOLVED_SDK%"

if not defined JAVA_HOME if exist "C:\Program Files\Eclipse Adoptium\jdk-17.0.10.7-hotspot\bin\java.exe" (
    set "JAVA_HOME=C:\Program Files\Eclipse Adoptium\jdk-17.0.10.7-hotspot"
)
if defined JAVA_HOME set "PATH=%JAVA_HOME%\bin;%PATH%"

if not exist "dist\android" mkdir dist\android
if not exist "dist\android\apk" mkdir dist\android\apk

echo Building dist\android\fetchit-android-arm64-v8a...
set CGO_ENABLED=0
set GOOS=linux
set GOARCH=arm64
set GOARM=
go build -ldflags "-s -w" -o dist\android\fetchit-android-arm64-v8a .
if errorlevel 1 exit /b 1

echo Building dist\android\fetchit-android-armeabi-v7a...
set GOARCH=arm
set GOARM=7
go build -ldflags "-s -w" -o dist\android\fetchit-android-armeabi-v7a .
if errorlevel 1 exit /b 1
set GOARM=

echo Building dist\android\fetchit-android-x86_64...
set GOARCH=amd64
go build -ldflags "-s -w" -o dist\android\fetchit-android-x86_64 .
if errorlevel 1 exit /b 1

echo Building dist\android\fetchit-android-x86...
set GOARCH=386
go build -ldflags "-s -w" -o dist\android\fetchit-android-x86 .
if errorlevel 1 exit /b 1

set GOOS=
set GOARCH=
set CGO_ENABLED=
set GOARM=

echo Preparing Android native runtime...
go run android/scripts/prepare_runtime.go
if errorlevel 1 exit /b 1

echo Building FetchIt Android APKs ^(version=%PKG_VERSION%, code=%VERSION_CODE%^)...
call "%~dp0android\gradlew.bat" -p "%~dp0android" test assembleRelease -PfetchitVersionName=%PKG_VERSION% -PfetchitVersionCode=%VERSION_CODE%
if errorlevel 1 exit /b 1

del /q dist\android\apk\*.apk >nul 2>&1
for %%A in (universal arm64-v8a armeabi-v7a x86_64 x86) do (
    set "SRC="
    if exist "android\app\build\outputs\apk\release\app-%%A-release.apk" set "SRC=android\app\build\outputs\apk\release\app-%%A-release.apk"
    if not defined SRC if exist "android\app\build\outputs\apk\release\app-%%A-release-unsigned.apk" set "SRC=android\app\build\outputs\apk\release\app-%%A-release-unsigned.apk"
    if not defined SRC (
        echo Error: missing built APK for ABI %%A
        exit /b 1
    )
    copy /y "!SRC!" "dist\android\apk\fetchit-%PKG_VERSION%-%%A.apk" >nul
    if errorlevel 1 exit /b 1
    echo Created dist\android\apk\fetchit-%PKG_VERSION%-%%A.apk
)

echo Done! APKs written to dist\android\apk\
