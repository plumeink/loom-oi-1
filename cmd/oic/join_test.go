package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
)

func TestJoinRequiresLocalConfirmation(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "device", "oic.yaml")
	bundle := filepath.Join(dir, "bundle.yaml")
	invite := filepath.Join(dir, "invite.json")
	const secret = "private-poll-token"
	body, _ := json.Marshal(map[string]any{"url": "https://example.invalid", "host_id": "host-1", "pairing_id": "join-1", "expires_at": time.Now().Add(time.Hour), "poll_token": secret})
	if err := os.WriteFile(invite, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, nil, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--config", config, "join", "--invite", invite, "--bundle", bundle}
	c, err := parse(args)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(t.TempDir(), "项目 空间")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	line := "\uFEFF\"" + project + "\"\r\n"
	for _, input := range []string{"", line, line + "机器\nn\nn\nn\nn\nn\n", line + "\n\n\n\n\n\n", line + "\nmaybe\n"} {
		var progress bytes.Buffer
		if err := c.join(strings.NewReader(input), io.Discard, &progress); err == nil || strings.Contains(err.Error()+progress.String(), secret) {
			t.Fatal("missing confirmation or disclosed credential")
		}
		if _, err := os.Stat(filepath.Dir(config)); !os.IsNotExist(err) {
			t.Fatal("unconfirmed join changed configuration")
		}
	}
	info, err := oic.ReadInvitation(invite)
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	defaults, err := c.promptWorkspace(strings.NewReader(line+"\n\n\n\n\ny\n"), io.Discard, info)
	if err != nil || defaults.name != host || defaults.autostart || defaults.write || !slices.Equal(defaults.apps, []string{"filesystem"}) || !strings.HasSuffix(defaults.root, "项目 空间") {
		t.Fatal(defaults, err)
	}
	var progress bytes.Buffer
	chosen, err := c.promptWorkspace(strings.NewReader(line+"我的机器\nY\nn\nyes\n是\ny\n"), &progress, info)
	if err != nil || chosen.name != "我的机器" || !chosen.autostart || !chosen.write || !slices.Equal(chosen.apps, []string{"filesystem", "skills"}) || !strings.Contains(progress.String(), "当前系统账户") {
		t.Fatal(chosen, err, progress.String())
	}
	if err := run(append(args, "--non-interactive"), io.Discard, io.Discard); err == nil {
		t.Fatal("join should require confirmation")
	}
}

func TestWorkspaceRootAvoidsPrivateFiles(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{".", filepath.Join(root, "absent"), root} {
		if _, err := workspaceRoot(path, filepath.Join(root, "missing", ".oic")); err == nil {
			t.Fatal(path)
		}
	}
	state := filepath.Join(root, ".oic", "project")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaceRoot(state, filepath.Dir(state)); err == nil {
		t.Fatal("state tree exposed")
	}
}

func TestFolderPickerOnlyForInteractiveBlank(t *testing.T) {
	if consoleFolderPicker(strings.NewReader("")) != nil {
		t.Fatal("reader is not a console")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if consoleFolderPicker(r) != nil {
		t.Fatal("piped input opened a dialog")
	}
	line := func(s string) func(string) (string, error) { return func(string) (string, error) { return s, nil } }
	dir := t.TempDir()
	cancel := func() (string, error) { return "", nil }
	if got, err := askDirectory(line(dir), cancel); err != nil || got != dir {
		t.Fatal(got, err)
	}
	if got, err := askDirectory(line(""), func() (string, error) { return dir, nil }); err != nil || got != dir {
		t.Fatal(got, err)
	}
	if _, err := askDirectory(line(""), cancel); err == nil {
		t.Fatal("cancel did not abort join")
	}
}
