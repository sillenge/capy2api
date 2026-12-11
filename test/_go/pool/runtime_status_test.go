package pool

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeWritesStatusOnlyOnChange(t *testing.T) {
	r := &runtime{
		options: Options{Data: t.TempDir()},
		engine:  &Engine{},
		pool:    &Pool{},
		port:    3000,
	}
	file := filepath.Join(r.options.Data, runtimeStatusName)
	write := func() os.FileInfo {
		t.Helper()
		if err := r.status(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	read := func() runtimeStatus {
		t.Helper()
		var status runtimeStatus
		if err := readJSON(file, &status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	initialFile := write()
	initial := read()
	if initial.Accounts == nil || initial.UpdatedAt == "" || initial.Port != 3000 {
		t.Fatalf("unexpected initial snapshot: %+v", initial)
	}
	if unchanged := write(); !os.SameFile(initialFile, unchanged) || read().UpdatedAt != initial.UpdatedAt {
		t.Fatal("unchanged status file was rewritten")
	}
	r.configurationError = true
	if changed := write(); os.SameFile(initialFile, changed) || !read().ConfigurationError {
		t.Fatal("status change was not published")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	write()
	if !read().ConfigurationError {
		t.Fatal("missing status file was not recreated")
	}
}
