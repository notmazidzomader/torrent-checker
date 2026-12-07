@echo off
rem Builds TorrentChecker.exe. Needs Go 1.22 or newer: https://go.dev/dl/
cd /d "%~dp0"
go build -trimpath -ldflags "-s -w -H windowsgui" -o TorrentChecker.exe . || exit /b 1
echo Built TorrentChecker.exe
