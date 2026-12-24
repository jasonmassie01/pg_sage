param(
    [Parameter(Mandatory)]
    [ValidateSet('Check', 'Copy', 'Clear')]
    [string]$Action,
    [Parameter(Mandatory)]
    [ValidatePattern('^[0-9a-f]{20}$')]
    [string]$DemoId
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$marker = "pg-sage-demo-$DemoId"
if ($Action -eq 'Clear') {
    # Keep the marker test and deletion inside a single clipboard lock. A slow
    # check must never erase an unrelated item copied between these operations.
    Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class DemoClipboardLock {
    [DllImport("user32.dll", SetLastError=true)]
    public static extern bool OpenClipboard(IntPtr window);
    [DllImport("user32.dll", SetLastError=true)]
    public static extern bool CloseClipboard();
    [DllImport("user32.dll", SetLastError=true)]
    public static extern bool IsClipboardFormatAvailable(uint format);
    [DllImport("user32.dll", SetLastError=true)]
    public static extern bool EmptyClipboard();
}
"@
    $format = [Windows.Forms.DataFormats]::GetFormat($marker).Id
    if (-not [DemoClipboardLock]::OpenClipboard([IntPtr]::Zero)) {
        throw "Clipboard is busy"
    }
    try {
        if ([DemoClipboardLock]::IsClipboardFormatAvailable($format) -and
            -not [DemoClipboardLock]::EmptyClipboard()) {
            throw "Unable to remove the demo clipboard item"
        }
    } finally {
        if (-not [DemoClipboardLock]::CloseClipboard()) {
            throw "Unable to release the clipboard"
        }
    }
    return
}
$item = [Windows.Forms.DataObject]::new()
$item.SetData($marker, $false, [IO.MemoryStream]::new([byte[]](1,0,0,0)))
foreach ($key in 'CanIncludeInClipboardHistory', 'CanUploadToCloudClipboard') {
    $item.SetData($key, $false, [IO.MemoryStream]::new([byte[]](0,0,0,0)))
}
$item.SetData('ExcludeClipboardContentFromMonitorProcessing', $false,
    [IO.MemoryStream]::new([byte[]](1,0,0,0)))
if ($Action -eq 'Check') {
    if (-not $item.GetDataPresent($marker)) { throw "Clipboard format unavailable" }
    return
}
$secret = [Console]::In.ReadToEnd()
if ($secret -cnotmatch '^[0-9a-f]{40}$') { throw "Invalid demo input" }
$item.SetText($secret, [Windows.Forms.TextDataFormat]::UnicodeText)
[Windows.Forms.Clipboard]::SetDataObject($item, $true, 6, 100)
