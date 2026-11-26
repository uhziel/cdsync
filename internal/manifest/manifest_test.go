package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func load(t *testing.T, path string) *Manifest {
	t.Helper()
	m, err := Load(path, "src", "bd:", "acct")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return m
}

func TestManifest_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	if _, ok := load(t, path).Get("a.txt"); ok {
		t.Fatal("空清单里不应该有记录")
	}

	m := load(t, path)
	if err := m.Put("a.txt", Entry{Size: 10, ModTime: 20}); err != nil {
		t.Fatal(err)
	}
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	got, ok := load(t, path).Get("a.txt")
	if !ok || got != (Entry{Size: 10, ModTime: 20}) {
		t.Fatalf("重新读取后得到 %+v, %v", got, ok)
	}
}

func TestManifest_AutoFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	m := load(t, path)
	for i := range autoFlushAfter {
		if err := m.Put(fmt.Sprint(i), Entry{}); err != nil {
			t.Fatal(err)
		}
	}
	// 没有显式 Flush，磁盘上也应该有记录。
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("累计 %d 条后应该已经落盘: %v", autoFlushAfter, err)
	}
	if _, ok := load(t, path).Get("199"); !ok {
		t.Fatal("落盘的内容缺少第 200 条记录")
	}
}

func TestManifest_RetainRemovesVanishedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	m := load(t, path)
	m.Put("keep.txt", Entry{})
	m.Put("gone.txt", Entry{})
	m.Touch("keep.txt")
	if n := m.Retain(); n != 1 {
		t.Fatalf("Retain 移除了 %d 条，want 1", n)
	}
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	again := load(t, path)
	if _, ok := again.Get("gone.txt"); ok {
		t.Fatal("源里已不存在的文件应该被移除")
	}
	if _, ok := again.Get("keep.txt"); !ok {
		t.Fatal("仍然存在的文件不应该被移除")
	}
}

func TestManifest_CorruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "", "", ""); err == nil {
		t.Fatal("清单损坏时应该报错，而不是当作空清单")
	}
}

func TestKey(t *testing.T) {
	a := Key("acct", "/src", "bd:")
	if a != Key("acct", "/src", "bd:") {
		t.Fatal("相同的部分应该得到相同的键")
	}
	if a == Key("acct2", "/src", "bd:") || a == Key("acct", "/src2", "bd:") || a == Key("acct", "/src", "bd:b") {
		t.Fatal("任何一部分不同都应该得到不同的键")
	}
	if a == Key("/src", "bd:", "acct") {
		t.Fatal("顺序不同不应该碰撞")
	}
}

func TestAcquireLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.lock")
	release, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("第二次加锁应该返回 ErrLocked，得到 %v", err)
	}
	release()
	// 释放后锁文件不该留在磁盘上，并且可以重新加锁。
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("释放后锁文件应该被删除，stat 得到 %v", err)
	}
	release, err = AcquireLock(path)
	if err != nil {
		t.Fatalf("释放后应该能重新加锁: %v", err)
	}
	release()
}
