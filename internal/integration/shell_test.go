//go:build oiapps

package integration

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestShellPackage(t *testing.T) {
	const config = `version: 1
channels:
  local-workstation: {expected_host_id: local-workstation, credential_env: OI_CHANNEL_TOKEN}
instance_grants:
  - {channel: local-workstation, app: shell, access: {credential_env: OI_WORKBENCH_TOKEN}, actions: [exec_command,write_stdin]}
`
	exe, dialect := "bash", "Bash"
	command := `sleep 0.4; [[ -n "$BASH_VERSION" ]] && printf 'shell-ok'`
	if runtime.GOOS == "windows" {
		exe, dialect = "pwsh", "PowerShell"
		command = `Start-Sleep -Milliseconds 400; if ($PSVersionTable.PSEdition -eq 'Core') { Write-Output 'shell-ok' }`
	}
	shell, err := exec.LookPath(exe)
	if err != nil {
		t.Fatal(err)
	}
	c, _, tools := startConfiguredApp(t, "shell", object{"shell_path": shell, "default_cwd": t.TempDir()}, []byte(config))
	if len(tools) != 2 {
		t.Fatalf("unexpected Shell tools: %v", tools)
	}
	for _, item := range tools {
		tool := item.(object)
		if !strings.Contains(tool["description"].(string), dialect) {
			t.Fatalf("tool %v does not advertise %s: %v", tool["name"], dialect, tool["description"])
		}
	}
	result := c.mcp("exec_command", object{"cmd": command, "yield_time_ms": 0})["structuredContent"].(object)
	session, ok := result["session_id"].(string)
	if !ok || session == "" {
		t.Fatalf("missing running shell session: %v", result)
	}
	final := c.mcp("write_stdin", object{"session_id": session, "yield_time_ms": 10000})["structuredContent"].(object)
	if final["exit_code"] != float64(0) || strings.TrimSpace(final["output"].(string)) != "shell-ok" {
		t.Fatalf("unexpected %s completion: %v", dialect, final)
	}
}
