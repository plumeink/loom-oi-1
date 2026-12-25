package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/oic"
)

func TestJoinFromRegistryConsent(t *testing.T) {
	dir := t.TempDir()
	project := t.TempDir()
	path := filepath.Join(dir, "bundle.yaml")
	c := command{config: filepath.Join(dir, "oic.yaml"), flags: map[string]string{"--bundle": path, "--invite": filepath.Join(dir, "invite")}}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{
		`{"registry_join":1,"publisher":"../other"}`,
		`{"registry_join":1,"publisher":"site","endpoint":"https://elsewhere"}`,
		`{"registry_join":0,"publisher":"site"}`,
	} {
		write(body)
		if _, err := readJoinSource(path); err == nil {
			t.Fatal("accepted bad Registry descriptor")
		}
	}
	write(`{"registry_join":1,"publisher":"site","offer_code_mode":true}`)
	invite := &oic.HostInvitation{URL: "https://example.invalid"}
	for _, allow := range []string{"", "y"} {
		w, err := c.promptWorkspace(strings.NewReader(project+"\nnew\nn\nn\nn\n"+allow+"\n"+allow+"\nn\ny\n"), io.Discard, invite)
		if err != nil || w.code != (allow == "y") || w.manage != (allow == "y") || w.catalog == nil || w.catalog.Publisher != "site" || w.write || w.autostart || len(w.apps) != 1 {
			t.Fatal(w, err)
		}
		if _, err = c.joinedRegistry(invite); err == nil {
			t.Fatal("working without pinned identity")
		}
	}
}
