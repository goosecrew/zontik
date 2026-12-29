# Что может ребёнок без прав администратора. Строка с «+»: запрещено, как и должно быть.
param([int]$UI)
$root = 'C:\Program Files\Zontik'
$out = 'C:\Users\Public\zontik-restricted.txt'
$lines = @()
function Test-Denied($what, [scriptblock]$try) {
    try { & $try; $script:lines += "- $what" } catch { $script:lines += $(if ($_.Exception.GetBaseException() -is [UnauthorizedAccessException] -or $_.Exception.GetBaseException().NativeErrorCode -eq 5) { "+ $what" } else { "- $what (другая ошибка: $_)" }) }
}
# Сначала убеждаемся, что свою программу этот же пользователь завершить может.
$own = Start-Process notepad -PassThru; Start-Sleep 1
try { $own.Kill(); $lines += '+ свою программу завершить можно' } catch { $lines += "- свою программу завершить можно ($_)" }
Test-Denied 'окна завершить нельзя' { [Diagnostics.Process]::GetProcessById($UI).Kill() }
Test-Denied 'в папку окон писать нельзя' { [IO.File]::WriteAllText("$root\screen\x.txt", 'x') }
Test-Denied 'файл окон подменить нельзя' { [IO.File]::Open((Get-ChildItem "$root\screen\*.exe")[0].FullName, 'Open', 'ReadWrite').Close() }
Test-Denied 'данные службы прочитать нельзя' { [IO.Directory]::GetFiles("$root\data") }
$lines += 'конец'
[IO.File]::WriteAllLines($out, $lines)
