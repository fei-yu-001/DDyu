@echo off
setlocal EnableExtensions
chcp 65001 >nul
cd /d "%~dp0"
title Grok Registrar

set "APP=%~dp0grok_register_ttk.py"
set "PYTHON="

rem Prefer a project virtual environment, then the Python available on PATH.
if exist "%~dp0.venv\Scripts\python.exe" set "PYTHON=%~dp0.venv\Scripts\python.exe"
if not defined PYTHON (
    for /f "delims=" %%P in ('where python 2^>nul') do if not defined PYTHON set "PYTHON=%%P"
)
if not defined PYTHON (
    for /f "delims=" %%P in ('where py 2^>nul') do if not defined PYTHON set "PYTHON=%%P"
)

if not defined PYTHON (
    echo [Grok] Python was not found.
    echo Install Python 3.12 or newer, then run this file again.
    pause
    exit /b 1
)
if not exist "%APP%" (
    echo [Grok] Cannot find grok_register_ttk.py in:
    echo %~dp0
    pause
    exit /b 1
)

set "PYTHONUTF8=1"
echo [Grok] Starting the desktop UI...
echo [Grok] Python: %PYTHON%
echo.
"%PYTHON%" "%APP%"
set "EXIT_CODE=%ERRORLEVEL%"

if not "%EXIT_CODE%"=="0" (
    echo.
    echo [Grok] The UI closed with exit code %EXIT_CODE%.
    echo Check the error above, then press any key to close this window.
    pause >nul
)
exit /b %EXIT_CODE%
