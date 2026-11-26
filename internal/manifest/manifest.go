// Package manifest 保存清单：上次成功复制时源目录里每个文件的样子。
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Entry 是一个文件被成功复制时的样子。
type Entry struct {
	Size    int64 `json:"size"`
	ModTime int64 `json:"mtime_ns"` // 修改时间，Unix 纳秒
}

type fileFormat struct {
	Source  string           `json:"source"`
	Dest    string           `json:"dest"`
	Account string           `json:"account"`
	Files   map[string]Entry `json:"files"`
}

// autoFlushAfter 是未落盘的变更每累计多少条就写一次盘。
const autoFlushAfter = 200

// Manifest 是一份清单。所有方法可并发调用。
type Manifest struct {
	path    string
	meta    fileFormat
	present map[string]struct{}

	mu    sync.Mutex
	dirty int
}

// Load 读取清单；文件不存在时返回空清单。
func Load(path, source, dest, account string) (*Manifest, error) {
	m := &Manifest{
		path: path,
		meta: fileFormat{
			Source:  source,
			Dest:    dest,
			Account: account,
			Files:   map[string]Entry{},
		},
		present: map[string]struct{}{},
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("清单文件 %s 已损坏: %w", path, err)
	}
	if f.Files == nil {
		f.Files = map[string]Entry{}
	}
	m.meta.Files = f.Files
	return m, nil
}

// Get 返回文件上次成功复制时的记录。
func (m *Manifest) Get(rel string) (Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.meta.Files[rel]
	return e, ok
}

// Touch 标记文件在本次扫描中存在。
func (m *Manifest) Touch(rel string) {
	m.mu.Lock()
	m.present[rel] = struct{}{}
	m.mu.Unlock()
}

// Put 记录一次成功的复制；每累计 autoFlushAfter 条写一次盘。
func (m *Manifest) Put(rel string, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.meta.Files[rel] = e
	m.dirty++
	if m.dirty%autoFlushAfter != 0 {
		return nil
	}
	return m.flushLocked()
}

// Retain 移除本次扫描中没有出现的文件的记录，返回移除的条数。
func (m *Manifest) Retain() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for rel := range m.meta.Files {
		if _, ok := m.present[rel]; !ok {
			delete(m.meta.Files, rel)
			removed++
		}
	}
	m.dirty += removed
	return removed
}

// Flush 把未落盘的变更写入磁盘。
func (m *Manifest) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.flushLocked()
}

func (m *Manifest) flushLocked() error {
	if m.dirty == 0 {
		return nil
	}
	data, err := json.MarshalIndent(m.meta, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(m.path, append(data, '\n')); err != nil {
		return err
	}
	m.dirty = 0
	return nil
}

// writeAtomic 先写临时文件再 rename，磁盘上因此要么是旧清单要么是新清单。
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // rename 成功后已是空操作
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
