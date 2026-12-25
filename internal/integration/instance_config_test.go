package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyw-ai/loom-oi/internal/ois"
)

// Ports and grants select real instances. An old aggregate configuration
// must fail at startup rather than silently broadening or dropping access.
func TestRejectSyntheticCatalog(t *testing.T) {
	for _, key := range []string{"services", "vmcps", "tools"} {
		t.Run(key, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ois.yaml")
			if err := os.WriteFile(path, []byte("version: 1\n"+key+": {}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			server, err := ois.New(path)
			if err == nil {
				server.Close()
				t.Fatalf("accepted %q", key)
			}
			if !strings.Contains(err.Error(), "field "+key+" not found") {
				t.Fatal(err)
			}
		})
	}
}
