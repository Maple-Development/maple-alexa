package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), settingsFile)
	if err := loadSettings(path); err != nil {
		t.Errorf("a missing file gave %v", err)
	}
	t.Setenv("MAPLE_TEST_SET", "mine")
	for _, name := range []string{"MAPLE_TEST_PLAIN", "MAPLE_TEST_QUOTED", "SHARE_ECHOS"} {
		t.Setenv(name, "")
	}
	text := "\ufeffMAPLE_TEST_PLAIN = https://x.example/?a=b \r\n\r\n# a note\r\nMAPLE_TEST_QUOTED=\"C:\\Program Files\\x\"\r\nMAPLE_TEST_SET=other\r\nSHARE_ECHOS=\"Living Room, Kitchen\"\r\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadSettings(path); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"MAPLE_TEST_PLAIN":  "https://x.example/?a=b",
		"MAPLE_TEST_QUOTED": `C:\Program Files\x`,
		"MAPLE_TEST_SET":    "mine",
		"SHARE_ECHOS":       "Living Room, Kitchen",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s is %q, wanted %q", name, got, want)
		}
	}
	if err := os.WriteFile(path, []byte("oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadSettings(path); err == nil {
		t.Error("accepted a broken line")
	}
}
