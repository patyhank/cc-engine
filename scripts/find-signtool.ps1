# Prints the newest x64 signtool.exe from the Windows SDK, or $env:SIGNTOOL when set.
if ($env:SIGNTOOL) { $env:SIGNTOOL; exit 0 }
$c = Get-ChildItem 'C:\Program Files (x86)\Windows Kits\10\bin\10.*\x64\signtool.exe' -ErrorAction SilentlyContinue |
  Sort-Object { [version]$_.Directory.Parent.Name } | Select-Object -Last 1
if ($c) { $c.FullName }
