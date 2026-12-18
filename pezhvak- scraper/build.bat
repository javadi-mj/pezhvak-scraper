@echo off
setlocal enabledelayedexpansion

echo ==================================================
echo   Pezhvak Scraper - Portable Windows Build Script
echo ==================================================
echo.

where go >nul 2>nul
if errorlevel 1 (
    echo [ERROR] Go 1.22+ is not installed or not in PATH.
    exit /b 1
)

where wails >nul 2>nul
if errorlevel 1 (
    echo [ERROR] Wails v2 CLI is not installed or not in PATH.
    echo         Install with: go install github.com/wailsapp/wails/v2/cmd/wails@v2.9.2
    exit /b 1
)

echo [1/3] Tidying Go module dependencies...
go mod tidy
if errorlevel 1 (
    echo [ERROR] go mod tidy failed.
    exit /b 1
)

echo [2/3] Running go vet...
go vet ./...
if errorlevel 1 (
    echo [ERROR] go vet reported issues.
    exit /b 1
)

echo [3/3] Building portable Windows executable...
wails build -clean -platform windows/amd64 -ldflags "-s -w -H windowsgui" -o PezhvakScraper.exe
if errorlevel 1 (
    echo [ERROR] Wails build failed.
    exit /b 1
)

if not exist "build\bin\PezhvakScraper.exe" (
    echo [ERROR] Expected output build\bin\PezhvakScraper.exe was not found.
    exit /b 1
)

for %%I in ("build\bin\PezhvakScraper.exe") do set "EXE_SIZE=%%~zI"
echo.
echo [SUCCESS] Build complete: build\bin\PezhvakScraper.exe (%EXE_SIZE% bytes)
echo.
endlocal