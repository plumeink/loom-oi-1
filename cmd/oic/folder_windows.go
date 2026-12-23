package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Use the system's built-in Windows Forms dialog. The script is static.
// The chosen directory is only ever received as UTF-8 data on stdout.
func consoleFolderPicker(in io.Reader) func() (string, error) {
	file, ok := in.(*os.File)
	var mode uint32
	if !ok || windows.GetConsoleMode(windows.Handle(file.Fd()), &mode) != nil {
		return nil
	}
	return func() (string, error) {
		dir, err := windows.GetSystemDirectory()
		if err != nil {
			return "", err
		}
		exe := filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe")
		const script = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$picker = [System.Windows.Forms.FolderBrowserDialog]::new()
try {
    $picker.Description = '选择要接入的工作区目录'
    $picker.ShowNewFolderButton = $false
    if ($picker.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) {
        [Console]::Write($picker.SelectedPath)
    }
} finally { $picker.Dispose() }
`
		data, err := exec.Command(exe, "-NoProfile", "-NoLogo", "-NonInteractive", "-STA", "-Command", script).Output()
		if err != nil {
			return "", fmt.Errorf("无法打开文件夹选择器，请直接输入绝对路径：%w", err)
		}
		return strings.TrimPrefix(string(data), "\uFEFF"), nil
	}
}
