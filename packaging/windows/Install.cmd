@echo off
setlocal EnableExtensions DisableDelayedExpansion
title MOS NodeControl Installer
cd /d "%~dp0" || exit /b 1
where ssh.exe >nul 2>nul || goto :missing
set "moshost="
for /f "usebackq delims=" %%H in (`powershell.exe -NoProfile -Command "Add-Type -AssemblyName Microsoft.VisualBasic; $h=[Microsoft.VisualBasic.Interaction]::InputBox('Enter the hostname or IPv4 address of the MOS test server.', 'Install MOS NodeControl'); if($h -match '^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$'){[Console]::WriteLine($h)}"`) do set "moshost=%%H"
if not defined moshost exit /b 0
echo Installing on %moshost%. Sign in to SSH as the MOS administrator when prompted.
ssh.exe -o ForwardAgent=no -o ClearAllForwardings=yes -o StrictHostKeyChecking=ask "root@%moshost%" "bash -s" < "%~dp0install-mos.sh"
if errorlevel 1 goto :failed
echo Open Plugins in MOS and select MOS NodeControl.
start "" "https://%moshost%/plugins"
pause
exit /b 0
:missing
echo Windows OpenSSH Client is required for this private installer. The published distribution uses MOS Hub.
goto :end
:failed
echo Installation did not finish. Read the message above before retrying.
:end
pause
exit /b 1
