package watcher

import (
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"os"
	"path/filepath"
	"testing"
)

func TestIncompleteCredentialScanRetainsMembership(t *testing.T) {
	for _, reload := range []bool{false, true} {
		t.Run(map[bool]string{false: "snapshot", true: "reload"}[reload], func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "auths")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "test.json")
			valid := []byte(`{"type":"gemini","email":"test@example.com","token":{"access_token":"test"}}`)
			write := func(data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			w := &Watcher{authDir: dir, config: &config.Config{AuthDir: dir}}
			scan := func() {
				if reload {
					w.reloadClients(true, nil, false)
				} else {
					w.refreshAuthState(false)
				}
			}
			write(valid)
			scan()
			if len(w.currentAuths) != 1 {
				t.Fatalf("initial auth count %d", len(w.currentAuths))
			}
			for _, bad := range [][]byte{nil, []byte(`{"type":`)} {
				write(bad)
				scan()
				if len(w.currentAuths) != 1 {
					t.Fatal("partial file removed credential")
				}
				write(valid)
				scan()
				if len(w.currentAuths) != 1 {
					t.Fatal("restored file did not recover")
				}
			}
			if err := os.Rename(dir, dir+".saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("not a directory"), 0600); err != nil {
				t.Fatal(err)
			}
			scan()
			if len(w.currentAuths) != 1 {
				t.Fatal("failed directory scan removed credential")
			}
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir+".saved", dir); err != nil {
				t.Fatal(err)
			}
			scan()
			if len(w.currentAuths) != 1 {
				t.Fatal("directory recovery lost credential")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			scan()
			if len(w.currentAuths) != 0 {
				t.Fatal("deleted credential retained")
			}
		})
	}
}
