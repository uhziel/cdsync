package baidu

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestToken_SaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", "token.json")
	in := &Token{
		AccessToken:  "at",
		RefreshToken: "rt",
		ExpiresAt:    time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
		AccountID:    "42",
	}
	if err := in.Save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("令牌文件权限是 %o, want 600", perm)
	}
	out, err := LoadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if *out != *in {
		t.Errorf("LoadToken = %+v, want %+v", out, in)
	}
}

func TestLoadToken_MissingFile(t *testing.T) {
	_, err := LoadToken(filepath.Join(t.TempDir(), "token.json"))
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("令牌文件不存在时应该得到 ErrNotLoggedIn，得到 %v", err)
	}
}
